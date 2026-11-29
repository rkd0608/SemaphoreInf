package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func runAppTest(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("sema-app app test", flag.ContinueOnError)
	path := flags.String("spec", "app.json", "app spec file")
	fixturePath := flags.String("fixture", "fixture.json", "ordered WebSocket request and expected response pairs")
	endpoint := flags.String("url", "", "complete session URL (defaults to the local gateway for this app)")
	timeout := flags.Duration("timeout", 10*time.Second, "time to connect and match every response (maximum 2m)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *timeout <= 0 || *timeout > 2*time.Minute {
		return errors.New("app test accepts options only and requires a positive timeout of at most 2m")
	}
	spec, err := appspec.Load(*path)
	if err != nil {
		return err
	}
	if spec.Protocol != "websocket" {
		return errors.New("app test currently supports WebSocket fixtures")
	}
	fixture, err := loadtest.LoadWebSocketFixture(*fixturePath)
	if err != nil {
		return err
	}
	local := os.Getenv("SEMA_APP_SESSION_TOKEN")
	if *endpoint == "" {
		*endpoint = "ws://127.0.0.1:8080/v1/apps/" + spec.Name + "/sessions"
		// `sema-app run` in this project shares the URL it serves on (it moves off a busy 8080).
		if raw, err := os.ReadFile(filepath.Join(filepath.Dir(*path), devURLFile)); err == nil {
			if shared := strings.TrimSpace(string(raw)); shared != "" {
				*endpoint = shared
			}
		}
		// `sema-app run` in this project shares its development session token here.
		if local == "" && os.Getenv("SEMA_SESSION_GRANT") == "" {
			if raw, err := os.ReadFile(filepath.Join(filepath.Dir(*path), devSessionFile)); err == nil {
				local = strings.TrimSpace(string(raw))
			}
		}
	}
	token, err := appTestCredential(*endpoint, local, os.Getenv("SEMA_SESSION_GRANT"))
	if err != nil {
		return err
	}
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(root, *timeout)
	defer cancel()
	client := hostedHTTPClient()
	defer client.CloseIdleConnections()
	result, err := fixture.Run(ctx, client, *endpoint, token)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func appTestCredential(endpoint, local, grant string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.Path == "" || u.User != nil || u.Fragment != "" {
		return "", errors.New("app test requires a complete WebSocket session URL without user info or a fragment")
	}
	var token string
	switch u.Scheme {
	case "ws":
		if !net.ParseIP(u.Hostname()).IsLoopback() {
			return "", errors.New("unencrypted app test URLs require a numeric loopback address")
		}
		if len(local) < 32 || strings.ContainsAny(local, "\r\n") {
			return "", errors.New("set SEMA_APP_SESSION_TOKEN to the local gateway token")
		}
		token = local
	case "wss":
		encoded, ok := strings.CutPrefix(grant, appcontrol.SessionGrantPrefix)
		if _, err := hex.DecodeString(encoded); !ok || len(encoded) != 64 || err != nil {
			return "", errors.New("set SEMA_SESSION_GRANT to a fresh one-use grant for the hosted app")
		}
		token = grant
	default:
		return "", errors.New("app test URL must use ws or wss")
	}
	if strings.Contains(u.Path, token) {
		return "", errors.New("session credentials belong in the process environment")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", errors.New("invalid WebSocket session URL query")
	}
	for key, values := range query {
		if strings.EqualFold(key, "session_grant") || strings.Contains(key, token) {
			return "", errors.New("session credentials belong in the process environment")
		}
		for _, value := range values {
			if strings.Contains(value, token) {
				return "", errors.New("session credentials belong in the process environment")
			}
		}
	}
	return token, nil
}
