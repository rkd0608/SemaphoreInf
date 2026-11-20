package sessionclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// ResumeCredential stays in the client until the current attachment is lost. A
// successful replacement returns a new credential for the same logical session.
type ResumeCredential struct {
	SessionID string
	Grant     string `json:"-"`
}

// DialResidentWebSocket requires the gateway to offer resident reconnect on the app.
func DialResidentWebSocket(ctx context.Context, endpoint, grant string, protocols ...string) (*websocket.Conn, ResumeCredential, error) {
	conn, response, err := dialGrantedWebSocket(ctx, endpoint, grant, protocols)
	if err != nil {
		return nil, ResumeCredential{}, err
	}
	return readResumeCredential(conn, response, ResumeCredential{})
}

// ResumeResidentWebSocket uses the same app's session endpoint on an authorized gateway.
// An HTTP 409 indicates detach is pending. HTTP 410 indicates the state is unavailable.
func ResumeResidentWebSocket(ctx context.Context, endpoint string, credential ResumeCredential, protocols ...string) (*websocket.Conn, ResumeCredential, error) {
	if !appcontrol.ValidSessionID(credential.SessionID) || !appcontrol.ValidResumeGrant(credential.Grant) {
		return nil, ResumeCredential{}, errors.New("valid resident resume credentials required")
	}
	u, err := url.Parse(endpoint)
	if err != nil || !strings.HasSuffix(u.Path, "/sessions") {
		return nil, ResumeCredential{}, errors.New("the app WebSocket session endpoint is required")
	}
	u.Path += "/" + credential.SessionID + "/resume"
	u.RawPath = ""
	conn, response, err := dialGatewayWebSocket(ctx, u.String(), credential.Grant, protocols)
	if err != nil {
		return nil, ResumeCredential{}, err
	}
	return readResumeCredential(conn, response, credential)
}

func readResumeCredential(conn *websocket.Conn, response *http.Response, previous ResumeCredential) (*websocket.Conn, ResumeCredential, error) {
	current := ResumeCredential{SessionID: response.Header.Get("X-Semaphore-Session-ID"), Grant: response.Header.Get(appcontrol.ResumeGrantHeader)}
	if response.Header.Get("Cache-Control") != "no-store" || !appcontrol.ValidSessionID(current.SessionID) || !appcontrol.ValidResumeGrant(current.Grant) ||
		(previous.SessionID != "" && (current.SessionID != previous.SessionID || current.Grant == previous.Grant)) {
		_ = conn.CloseNow()
		return nil, ResumeCredential{}, errors.New("gateway did not return a valid resident session receipt")
	}
	return conn, current, nil
}
