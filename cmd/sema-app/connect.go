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
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

const defaultConnectMessage = "hello from sema-app connect"

// connectOptions describe one try of a deployed app (Plan 26 J5). The app's bytes are opaque:
// connect sends what it is given and prints what comes back, with no model or format knowledge.
type connectOptions struct {
	gateway     string // https origin of the gateway (or loopback http)
	app         string
	protocol    string // websocket or http_stream
	path        string // http_stream: the app's own path, e.g. /v1/completions
	contentType string
	message     []byte // websocket: one text message to send
	body        []byte // http_stream: request body; empty sends a GET
	timeout     time.Duration
}

// connectResult is what the client observed: the session, when the first byte came back and
// the total, each measured from just before admission.
type connectResult struct {
	App         string        `json:"app"`
	Transport   string        `json:"transport"`
	SessionID   string        `json:"session_id"`
	Status      int           `json:"status,omitempty"`
	Grant       time.Duration `json:"grant_ns"`
	FirstOutput time.Duration `json:"first_output_ns"`
	Total       time.Duration `json:"total_ns"`
	Bytes       int64         `json:"bytes"`
	Chunks      int           `json:"chunks"`
	// Attempts counts session grants minted: one per connection attempt, so 2 or more means
	// the gateway was retried. Kept out of JSON so machine output stays unchanged.
	Attempts int `json:"-"`
}

func runConnectFlow(ctx context.Context, opts connectOptions, mint sessionclient.GrantSource, out, diag io.Writer) (connectResult, error) {
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	result := connectResult{App: opts.app, Transport: opts.protocol}
	gateway, err := url.Parse(opts.gateway)
	if err != nil || gateway.Hostname() == "" {
		return result, fmt.Errorf("invalid gateway %q", opts.gateway)
	}
	var grantTime time.Duration
	timedMint := func(ctx context.Context) (string, error) {
		started := time.Now()
		grant, err := mint(ctx)
		grantTime += time.Since(started)
		result.Attempts++
		if err != nil {
			return "", fmt.Errorf("get a session grant: %w", err)
		}
		return grant, nil
	}
	switch opts.protocol {
	case "websocket":
		err = connectWebSocket(ctx, gateway, opts, timedMint, &result, out)
	case "http_stream":
		err = connectHTTPStream(ctx, gateway, opts, timedMint, &result, out)
	case "webrtc":
		return result, errors.New("WebRTC needs a browser for media; open the app in the console (sema-app console) to try it")
	default:
		return result, fmt.Errorf("connect does not know the %q transport", opts.protocol)
	}
	result.Grant = grantTime
	if err != nil {
		return result, err
	}
	printConnectSummary(diag, result)
	return result, nil
}

func connectWebSocket(ctx context.Context, gateway *url.URL, opts connectOptions, mint sessionclient.GrantSource, result *connectResult, out io.Writer) error {
	endpoint := *gateway
	switch endpoint.Scheme {
	case "https":
		endpoint.Scheme = "wss"
	case "http":
		endpoint.Scheme = "ws"
	}
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/v1/apps/" + url.PathEscape(opts.app) + "/sessions"
	started := time.Now()
	conn, id, _, err := sessionclient.DialWebSocketRetrying(ctx, endpoint.String(), mint)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", opts.app, err)
	}
	defer func() { _ = conn.CloseNow() }()
	result.SessionID = id
	if err := conn.Write(ctx, websocket.MessageText, opts.message); err != nil {
		return fmt.Errorf("send to %s: %w", opts.app, err)
	}
	kind, data, err := conn.Read(ctx)
	if err != nil {
		state, reason := sessionclient.CloseOutcome(err)
		return fmt.Errorf("%s sent no reply (%s: %s)", opts.app, state, reason)
	}
	result.FirstOutput = time.Since(started)
	result.Bytes, result.Chunks = int64(len(data)), 1
	if kind == websocket.MessageBinary {
		_, err = fmt.Fprintf(out, "(%d binary bytes)\n", len(data))
	} else {
		_, err = fmt.Fprintf(out, "%s\n", data)
	}
	result.Total = time.Since(started)
	_ = conn.Close(websocket.StatusNormalClosure, "")
	return err
}

func connectHTTPStream(ctx context.Context, gateway *url.URL, opts connectOptions, mint sessionclient.GrantSource, result *connectResult, out io.Writer) error {
	endpoint := *gateway
	if endpoint.Scheme == "wss" {
		endpoint.Scheme = "https"
	}
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + "/v1/apps/" + url.PathEscape(opts.app)
	method := http.MethodGet
	var body io.Reader
	if len(opts.body) > 0 {
		method, body = http.MethodPost, bytes.NewReader(opts.body)
	}
	grant, err := mint(ctx)
	if err != nil {
		return err
	}
	started := time.Now()
	response, id, err := sessionclient.StreamHTTP(ctx, endpoint.String(), grant, method, opts.path, opts.contentType, body)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", opts.app, err)
	}
	defer func() { _ = response.Body.Close() }()
	result.SessionID, result.Status = id, response.StatusCode
	buffer := make([]byte, 32*1024)
	for {
		n, readErr := response.Body.Read(buffer)
		if n > 0 {
			if result.Bytes == 0 {
				result.FirstOutput = time.Since(started)
			}
			result.Bytes += int64(n)
			result.Chunks++
			if _, err := out.Write(buffer[:n]); err != nil {
				return err
			}
			if f, ok := out.(interface{ Sync() error }); ok {
				_ = f.Sync()
			}
		}
		if readErr != nil {
			result.Total = time.Since(started)
			if !errors.Is(readErr, io.EOF) {
				return fmt.Errorf("the stream from %s ended early: %w", opts.app, readErr)
			}
			break
		}
	}
	if response.StatusCode >= 400 {
		return fmt.Errorf("%s answered HTTP %d", opts.app, response.StatusCode)
	}
	return nil
}

func ms(d time.Duration) string {
	if d >= time.Second {
		return fmt.Sprintf("%.2f s", d.Seconds())
	}
	return fmt.Sprintf("%d ms", d.Milliseconds())
}

// connectGateway: SEMA_GATEWAY_URL when set, else the API origin, which hosted Semaphore
// serves the session routes on (the public edge routes them by path).
func connectGateway(env, base string) string {
	gateway := strings.TrimRight(strings.TrimSpace(env), "/")
	if gateway == "" {
		return strings.TrimRight(base, "/")
	}
	if rest, ok := strings.CutPrefix(gateway, "wss://"); ok {
		return "https://" + rest
	}
	if rest, ok := strings.CutPrefix(gateway, "ws://"); ok {
		return "http://" + rest
	}
	return gateway
}

// runConnect is `sema-app connect`: try the project's deployed app once through a fresh
// one-use session grant, print its reply and the timings.
func runConnect(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app connect", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	org := flags.String("org", "", "organization (default: the one chosen at sign-in)")
	app := flags.String("app", "", "app name (default: the project's app.json)")
	message := flags.String("message", defaultConnectMessage, "WebSocket: the text message to send")
	path := flags.String("path", "", "HTTP streaming: the app's path (default: app.json's path)")
	body := flags.String("body", "", "HTTP streaming: the request body; @FILE reads a file")
	contentType := flags.String("content-type", "application/json", "HTTP streaming: the body's content type")
	timeout := flags.Duration("timeout", 2*time.Minute, "how long to wait for admission and the full reply")
	jsonOutput := jsonOutputFlag(flags)
	if err := parseAutomationFlags(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *timeout <= 0 {
		return usageError("usage: sema-app connect [--message TEXT | --body JSON|@FILE [--path /p]] [--app NAME] [--timeout 2m]")
	}
	base := apiBase()
	if base == "" {
		return usageError("no API origin. Sign in once with sema-app auth login, or set SEMA_API_URL")
	}
	opts := connectOptions{app: *app, path: *path, contentType: *contentType, message: []byte(*message), timeout: *timeout}
	project, found, err := workingProject()
	if err != nil {
		return err
	}
	if found {
		raw, err := os.ReadFile(project.path)
		if err != nil {
			return err
		}
		var fields struct {
			Name, Protocol, Path string
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			return errors.New("app.json is not valid JSON")
		}
		if opts.app == "" {
			opts.app = fields.Name
		}
		opts.protocol = fields.Protocol
		if opts.path == "" && fields.Protocol == "http_stream" {
			opts.path = fields.Path
		}
	}
	if opts.app == "" {
		return usageError("connect needs --app (or run it inside the app's project)")
	}
	if opts.protocol == "" {
		opts.protocol = "websocket"
		if *body != "" || *path != "" {
			opts.protocol = "http_stream"
		}
	}
	if *body != "" {
		if file, ok := strings.CutPrefix(*body, "@"); ok {
			opts.body, err = os.ReadFile(file)
			if err != nil {
				return err
			}
		} else {
			opts.body = []byte(*body)
		}
	}
	chosen := orgFor(*org, base)
	if chosen == "" {
		return errors.New("no organization chosen. Run sema-app auth login, or sema-app org use ORG_ID")
	}
	opts.gateway = connectGateway(os.Getenv("SEMA_GATEWAY_URL"), base)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, token, err := organizationAPIClient(ctx, base, os.Getenv("SEMA_API_KEY"), osCLICredentials{})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	mint, cleanup, err := connectGrantSource(ctx, client, base, chosen, opts.app, token)
	if err != nil {
		return err
	}
	defer cleanup()
	diag := io.Writer(os.Stderr)
	sink := out
	if *jsonOutput {
		sink = io.Discard
	}
	result, err := runConnectFlow(ctx, opts, mint, sink, diag)
	if err != nil {
		return err
	}
	if *jsonOutput {
		return json.NewEncoder(out).Encode(result)
	}
	return nil
}

const connectKeySeconds = 300

// connectGrantSource returns how connect gets one-use session grants. Only an app's session key
// can mint them, by design. A session key in SEMA_API_KEY (CI) mints directly. A person gets a
// 5-minute key limited to this app, which is revoked when connect ends; both are audited.
func connectGrantSource(ctx context.Context, client *http.Client, base, org, app, token string) (sessionclient.GrantSource, func(), error) {
	root := base + "/v1/orgs/" + url.PathEscape(org)
	mintWith := func(key string) sessionclient.GrantSource {
		return func(ctx context.Context) (string, error) {
			data, err := requestCLIAPI(ctx, client, http.MethodPost, root+"/apps/"+url.PathEscape(app)+"/session-grants", key, map[string]int{"max_duration_s": 0}, "", true)
			if err != nil {
				return "", err
			}
			var reply struct {
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			if err := json.Unmarshal(data, &reply); err != nil || reply.Data.Token == "" {
				return "", errors.New("the API returned an invalid session grant")
			}
			return reply.Data.Token, nil
		}
	}
	if strings.HasPrefix(os.Getenv("SEMA_API_KEY"), "svc_") {
		return mintWith(token), func() {}, nil
	}
	data, err := requestCLIAPI(ctx, client, http.MethodPost, root+"/keys", token, map[string]any{
		"name": "sema-app-connect", "app": app, "scopes": []string{"sessions:mint"}, "ttl_seconds": connectKeySeconds,
	}, "", true)
	var status cliHTTPError
	if errors.As(err, &status) && status.status == http.StatusForbidden {
		return nil, nil, errors.New("trying an app needs an owner, admin or developer of the organization (to create a short-lived session key), or a sessions:mint key in SEMA_API_KEY")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("create a short-lived session key: %w", err)
	}
	var key struct {
		Data struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &key); err != nil || key.Data.ID == "" || key.Data.Token == "" {
		return nil, nil, errors.New("the API returned an invalid session key")
	}
	cleanup := func() {
		revoke, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := requestCLIAPI(revoke, client, http.MethodDelete, root+"/keys/"+url.PathEscape(key.Data.ID), token, nil, "", true); err != nil {
			say(os.Stderr, "warning: could not revoke the short-lived session key %s (it expires in %d s): %v", key.Data.ID, connectKeySeconds, err)
		}
	}
	return mintWith(key.Data.Token), cleanup, nil
}
