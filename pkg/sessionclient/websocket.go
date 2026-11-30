// Package sessionclient connects end-user clients to the platform session gateway.
package sessionclient

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

const (
	Ready        = "ready"
	Disconnected = "disconnected"
	Reconnecting = "reconnecting"
	StateLost    = "state_lost"
)

type UpgradeError struct {
	Status     int
	Code       string
	RetryAfter time.Duration
	// SessionID names the session a refusal after admission ended; empty when none existed.
	SessionID string
}

func (e UpgradeError) Error() string {
	return fmt.Sprintf("WebSocket upgrade returned HTTP %d", e.Status)
}

// DialWebSocket opens an opaque app connection using a freshly issued one-use grant.
// The caller owns the connection and supplies the app's message and subprotocol formats.
func DialWebSocket(ctx context.Context, endpoint, grant string, protocols ...string) (*websocket.Conn, string, error) {
	conn, id, _, err := DialWebSocketHeader(ctx, endpoint, grant, protocols...)
	return conn, id, err
}

// DialWebSocketHeader is DialWebSocket that also returns the gateway's upgrade response
// headers, such as a benchmark gateway's Server-Timing.
func DialWebSocketHeader(ctx context.Context, endpoint, grant string, protocols ...string) (*websocket.Conn, string, http.Header, error) {
	conn, response, err := dialGrantedWebSocket(ctx, endpoint, grant, protocols)
	if err != nil {
		return nil, "", nil, err
	}
	id := response.Header.Get("X-Semaphore-Session-ID")
	if !appcontrol.ValidSessionID(id) {
		_ = conn.CloseNow()
		return nil, "", nil, errors.New("gateway did not return a valid session ID")
	}
	return conn, id, response.Header, nil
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
		HTTPClient: &client, HTTPHeader: AdmissionHeaders(ctx, "Bearer "+credential), Subprotocols: protocols,
	})
	if err != nil {
		if response != nil {
			return nil, nil, RefusalFrom(response)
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

// MaxWaitHeader carries the client's admission deadline to the gateway (ADR-090).
const MaxWaitHeader = "Sema-Max-Wait-Ms"

// AdmissionHeaders returns the request headers for a session upgrade: the authorization, and
// the time left on ctx as the admission deadline, so the gateway refuses before the client
// gives up rather than admitting a session nobody is waiting for.
func AdmissionHeaders(ctx context.Context, authorization string) http.Header {
	headers := make(http.Header)
	if authorization != "" {
		headers.Set("Authorization", authorization)
	}
	if deadline, ok := ctx.Deadline(); ok {
		if left := time.Until(deadline) - admissionMargin; left >= time.Millisecond {
			headers.Set(MaxWaitHeader, strconv.FormatInt(left.Milliseconds(), 10))
		}
	}
	return headers
}

// admissionMargin leaves time for the upgrade response to arrive before the client's deadline.
const admissionMargin = 500 * time.Millisecond

// RefusalFrom reads a refused upgrade: its status and, for a typed refusal, the reason
// code and the server's Retry-After. It closes the response body.
func RefusalFrom(response *http.Response) UpgradeError {
	refused := UpgradeError{Status: response.StatusCode}
	if id := response.Header.Get("X-Semaphore-Session-ID"); appcontrol.ValidSessionID(id) {
		refused.SessionID = id
	}
	if seconds, err := strconv.Atoi(strings.TrimSpace(response.Header.Get("Retry-After"))); err == nil && seconds > 0 && seconds <= 3600 {
		refused.RetryAfter = time.Duration(seconds) * time.Second
	}
	if response.Body != nil {
		var body struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(response.Body, 4<<10)).Decode(&body) == nil && validRefusalCode(body.Code) {
			refused.Code = body.Code
		}
		_ = response.Body.Close()
	}
	return refused
}

func validRefusalCode(code string) bool {
	return code == appcontrol.CapacityBusy || code == appcontrol.CapacityStarting || code == appcontrol.AdmissionOverloaded
}
