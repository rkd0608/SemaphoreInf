package appauth

import (
	"encoding/base64"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	CLILoginPath    = "/v1/auth/cli/login"
	CLIExchangePath = "/v1/auth/cli/exchange"
	CLICallbackPath = "/callback"
	SessionPath     = "/v1/auth/session"
	LogoutPath      = "/v1/auth/logout"
	SessionsPath    = "/v1/auth/sessions"
	CLITokenPrefix  = "cli_"
	CLISignInDenied = "sign_in_denied"
)

type CLIExchange struct {
	Code        string `json:"code"`
	Verifier    string `json:"code_verifier"`
	RedirectURI string `json:"redirect_uri"`
	// Device optionally labels the session for `auth sessions` (ADR-097).
	Device string `json:"device,omitempty"`
}

type CLISession struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// HTTPSOrigin accepts an exact origin, with an optional explicit port.
func HTTPSOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && raw == "https://"+u.Host
}

func LoopbackRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "127.0.0.1" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port > 0 && port <= 65535 &&
		raw == "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port))+CLICallbackPath
}

// ValidNonce checks the canonical encoding of a random 32-byte value or S256 challenge.
func ValidNonce(value string) bool {
	if len(value) != 43 {
		return false
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(data) == 32
}

func ValidCLIToken(token string) bool {
	value, ok := strings.CutPrefix(token, CLITokenPrefix)
	return ok && ValidNonce(value)
}
