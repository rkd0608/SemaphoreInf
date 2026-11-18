package appcontrol

import (
	"errors"
	"time"
)

// AttachTicketPrefix marks a one-use WebRTC attach ticket (CORE-03c). Like a session grant it
// is a bearer credential: the platform stores only its hash.
const AttachTicketPrefix = "wa_"

// WebRTCAttachWindow is how long a client has to attach to an admitted WebRTC session.
const WebRTCAttachWindow = 30 * time.Second

var (
	// ErrWrongTransport refuses a session endpoint that does not match the app's protocol.
	ErrWrongTransport = errors.New("app transport does not match this session endpoint")
	// ErrRelayUnavailable reports that session relay setup failed; the hold was released.
	ErrRelayUnavailable = errors.New("session relay unavailable")
)

// AdmittedRefusal is a refusal of a session that was already admitted (it holds an ID and
// appears in the usage export as unconnected). The refusal names the session so the client
// can match that record to its attempt.
type AdmittedRefusal struct {
	SessionID string
	Err       error
}

func (e *AdmittedRefusal) Error() string { return e.Err.Error() }
func (e *AdmittedRefusal) Unwrap() error { return e.Err }

// ICEServer and ICEConfiguration use the browser RTCConfiguration member names, so a client
// can pass the configuration to RTCPeerConnection unchanged.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

type ICEConfiguration struct {
	ICEServers         []ICEServer `json:"iceServers"`
	ICETransportPolicy string      `json:"iceTransportPolicy,omitempty"`
}

// WebRTCSession is an admitted, not yet attached WebRTC session. The slot is held until a
// gateway claims AttachTicket once before AttachExpiresAt, or the hold is released.
type WebRTCSession struct {
	SessionID       string
	AttachTicket    string
	AttachExpiresAt time.Time
	ICE             ICEConfiguration
	MaxDuration     time.Duration
	ResumeGrant     string
}
