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
	// Device sign-in through the console (ADR-098).
	CLIDevicePath       = "/v1/auth/cli/device"
	CLIDeviceTokenPath  = "/v1/auth/cli/device/token"
	CLIDeviceDecidePath = "/v1/auth/cli/device/decide"
	// ConsoleAuthorizePath is the console page where a person approves a CLI's code.
	ConsoleAuthorizePath = "/cli/authorize"
	CLITokenPrefix       = "cli_"
	CLISignInDenied      = "sign_in_denied"
)

type CLIExchange struct {
	Code        string `json:"code"`
	Verifier    string `json:"code_verifier"`
	RedirectURI string `json:"redirect_uri"`
	// Device optionally labels the session for `auth sessions` (ADR-097).
	Device string `json:"device,omitempty"`
}

// CLIDeviceStart asks for a sign-in code; Device labels the session it will create.
type CLIDeviceStart struct {
	Device string `json:"device,omitempty"`
}

// CLIDeviceGrant is the code a person approves in the console, and the CLI's secret code to
// poll with.
type CLIDeviceGrant struct {
	DeviceCode              string    `json:"device_code"`
	UserCode                string    `json:"user_code"`
	VerificationURI         string    `json:"verification_uri"`
	VerificationURIComplete string    `json:"verification_uri_complete"`
	ExpiresAt               time.Time `json:"expires_at"`
	IntervalSeconds         int       `json:"interval_s"`
}

// CLIDevicePoll asks whether the code was approved.
type CLIDevicePoll struct {
	DeviceCode string `json:"device_code"`
}

// CLIDeviceDecision approves or denies a code, from the console.
type CLIDeviceDecision struct {
	UserCode string `json:"user_code"`
	Approve  bool   `json:"approve"`
}

// ValidDeviceCode checks the CLI's secret polling code: dc_ and 43 base64url characters.
func ValidDeviceCode(code string) bool {
	value, ok := strings.CutPrefix(code, "dc_")
	return ok && ValidNonce(value)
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
