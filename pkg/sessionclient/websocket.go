// Package sessionclient connects end-user clients to the platform session gateway.
package sessionclient

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const (
	Ready        = "ready"
	Disconnected = "disconnected"
	Reconnecting = "reconnecting"
	StateLost    = "state_lost"
)

type UpgradeError struct{ Status int }

func (e UpgradeError) Error() string {
	return fmt.Sprintf("WebSocket upgrade returned HTTP %d", e.Status)
}

// DialWebSocket opens an opaque app connection using a freshly issued one-use grant.
// The caller owns the connection and supplies the app's message and subprotocol formats.
func DialWebSocket(ctx context.Context, endpoint, grant string, protocols ...string) (*websocket.Conn, string, error) {
	conn, response, err := dialGrantedWebSocket(ctx, endpoint, grant, protocols)
	if err != nil {
		return nil, "", err
	}
	id := response.Header.Get("X-Semaphore-Session-ID")
	if !appcontrol.ValidSessionID(id) {
		_ = conn.CloseNow()
		return nil, "", errors.New("gateway did not return a valid session ID")
	}
	return conn, id, nil
}

func dialGrantedWebSocket(ctx context.Context, endpoint, grant string, protocols []string) (*websocket.Conn, *http.Response, error) {
	body, ok := strings.CutPrefix(grant, appcontrol.SessionGrantPrefix)
	_, err := hex.DecodeString(body)
	if !ok || len(body) != 64 || err != nil {
		return nil, nil, errors.New("a one-use session grant is required")
	}
	return dialGatewayWebSocket(ctx, endpoint, grant, protocols)
}

func dialGatewayWebSocket(ctx context.Context, endpoint, credential string, protocols []string) (*websocket.Conn, *http.Response, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "wss" && (u.Scheme != "ws" || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, nil, errors.New("gateway must use wss or numeric loopback ws")
	}
	for _, protocol := range protocols {
		if strings.HasPrefix(strings.ToLower(protocol), "sema-") {
			return nil, nil, errors.New("app subprotocols must not use the reserved sema- prefix")
		}
	}
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	conn, response, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient: &client, HTTPHeader: http.Header{"Authorization": {"Bearer " + credential}}, Subprotocols: protocols,
	})
	if err != nil {
		if response != nil {
			if response.Body != nil {
				_ = response.Body.Close()
			}
			return nil, nil, UpgradeError{Status: response.StatusCode}
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errors.New("could not connect to the WebSocket session endpoint")
	}
	return conn, response, nil
}

// CloseOutcome translates only known close reasons for safe display. An interrupted
// connection is ambiguous until the authority reports loss or the caller opens a new session.
func CloseOutcome(err error) (state, reason string) {
	var closeErr websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case websocket.StatusInternalError:
			switch closeErr.Reason {
			case "authority_lost", "gateway_lost", "replica_lost", appcontrol.ResidentReattachFailed:
				return StateLost, closeErr.Reason
			}
		case websocket.StatusNormalClosure:
			if closeErr.Reason == appcontrol.EndedByOrg {
				return Disconnected, appcontrol.EndedByOrg
			}
			return Disconnected, "closed"
		case websocket.StatusGoingAway:
			if closeErr.Reason == "gateway_shutdown" {
				return Disconnected, closeErr.Reason
			}
		case websocket.StatusPolicyViolation:
			if closeErr.Reason == "idle_timeout" || closeErr.Reason == "max_duration" {
				return Disconnected, closeErr.Reason
			}
		}
	}
	return Disconnected, "connection_lost"
}
