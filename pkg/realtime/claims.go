package realtime

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Headers the gateway sets on the upstream dial of an adapter app (ADR-151 §9.1). Any
// client-supplied header with these names is dropped; the dial builds its headers afresh.
const (
	ClaimsHeader       = "Semafore-Session-Claims"
	ControlTokenHeader = "Semafore-Control-Token"
)

// ControlPath is the adapter's control route on the replica (§9.2). The adapter reserves the
// /_semafore/ prefix.
const ControlPath = "/_semafore/v1/control"

// MaxClaimsHeaderBytes bounds the encoded claims header (16 KiB).
const MaxClaimsHeaderBytes = 16 << 10

// ClaimsVersion is the claims and control schema version, "v".
const ClaimsVersion = 1

// Transport is how the client reached the session.
type Transport string

const (
	TransportWebSocket Transport = "websocket"
	TransportWebRTC    Transport = "webrtc"
)

// Limits are the limits that apply to this session.
type Limits struct {
	MaxSessionSeconds        int       `json:"max_session_seconds"`
	IdleTimeoutSeconds       int       `json:"idle_timeout_seconds"`
	FirstEventTimeoutSeconds int       `json:"first_event_timeout_seconds"`
	EndsAt                   time.Time `json:"ends_at"`
}

// Billing is informational: the container never bills.
type Billing struct {
	Metered bool `json:"metered"`
}

// Claims are what the gateway tells the adapter at attach (§9.1). They never carry org ids,
// key ids, prices or balances.
type Claims struct {
	V             int             `json:"v"`
	SessionID     string          `json:"session_id"`
	ModelRef      string          `json:"model_ref"`
	ResolvedModel string          `json:"resolved_model"`
	Credential    CredentialKind  `json:"credential"`
	Purpose       Purpose         `json:"purpose"`
	EndUserID     string          `json:"end_user_id,omitempty"`
	Transport     Transport       `json:"transport"`
	Limits        Limits          `json:"limits"`
	Preset        json.RawMessage `json:"preset"`
	Locked        []string        `json:"locked"`
	Billing       Billing         `json:"billing"`
	// Simulate is a test grant's x_semafore.simulate, passed to the adapter unchanged (an
	// outcome name or object, Plan 39 §9a). Only test sessions carry it.
	Simulate json.RawMessage `json:"simulate,omitempty"`
}

// ErrClaimsTooLarge means the encoded claims exceed MaxClaimsHeaderBytes.
var ErrClaimsTooLarge = errors.New("realtime: session claims exceed 16 KiB encoded")

// EncodeClaims returns the header value: base64url without padding of the claims JSON. An
// empty preset is sent as {} and empty locked as [].
func EncodeClaims(c Claims) (string, error) {
	c.V = ClaimsVersion
	if len(c.Preset) == 0 {
		c.Preset = json.RawMessage("{}")
	}
	if c.Locked == nil {
		c.Locked = []string{}
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("realtime: encode claims: %w", err)
	}
	if base64.RawURLEncoding.EncodedLen(len(data)) > MaxClaimsHeaderBytes {
		return "", ErrClaimsTooLarge
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// DecodeClaims reverses EncodeClaims. The gateway never needs it; adapters and tests do.
func DecodeClaims(value string) (Claims, error) {
	if len(value) > MaxClaimsHeaderBytes {
		return Claims{}, ErrClaimsTooLarge
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return Claims{}, fmt.Errorf("realtime: decode claims: %w", err)
	}
	var c Claims
	if err := json.Unmarshal(data, &c); err != nil {
		return Claims{}, fmt.Errorf("realtime: decode claims: %w", err)
	}
	return c, nil
}

// NewControlToken returns 32 random bytes, hex encoded: the per-session proof on control
// messages.
func NewControlToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("realtime: control token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ControlType is a control message's type (§9.2).
type ControlType string

const (
	ControlGoingAway  ControlType = "going_away"
	ControlCreditsLow ControlType = "credits_low"
	ControlEnding     ControlType = "ending"
)

// End and going-away reasons (§8.2, §8.3). Most end reasons already exist in the gateway; these
// are the ones /v1/realtime adds or sends to the adapter.
const (
	ReasonMaxDuration        = "max_duration"
	ReasonIdleTimeout        = "idle_timeout"
	ReasonDrain              = "drain"
	ReasonGatewayShutdown    = "gateway_shutdown"
	ReasonInsufficientCredit = "insufficient_credit"
	ReasonModelError         = "model_error"
	ReasonUnjoined           = "unjoined"
	// ReasonBillingUnavailable ends a paying session whose accruals kept failing past the
	// gateway's cap (hardening 2026-12-17): the ledger could not be charged, so the session
	// does not run on unbilled.
	ReasonBillingUnavailable = "billing_unavailable"
)

// ControlMessage is POSTed as JSON to ControlPath with ControlTokenHeader. Advisory: the
// gateway enforces on its own clock whether or not it was delivered. MessageID is per-session
// monotonic and repeated on retries; the adapter de-duplicates by it.
type ControlMessage struct {
	V          int         `json:"v"`
	MessageID  string      `json:"message_id"`
	SessionID  string      `json:"session_id"`
	Type       ControlType `json:"type"`
	Reason     string      `json:"reason,omitempty"`
	Deadline   *time.Time  `json:"deadline,omitempty"`
	TimeLeftMS *int64      `json:"time_left_ms,omitempty"`
}
